package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// dapConn implements the Content-Length framed JSON transport used by the
// Debug Adapter Protocol.
type dapConn struct {
	in  *bufio.Reader
	out io.Writer
	mu  sync.Mutex
	seq int
}

type dapMessage map[string]interface{}

func (c *dapConn) read() (dapMessage, error) {
	contentLen := -1
	for {
		line, err := c.in.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "content-length:") {
			n, err := strconv.Atoi(strings.TrimSpace(line[len("content-length:"):]))
			if err != nil {
				return nil, err
			}
			contentLen = n
		}
	}
	if contentLen < 0 {
		return nil, fmt.Errorf("missing Content-Length")
	}
	buf := make([]byte, contentLen)
	if _, err := io.ReadFull(c.in, buf); err != nil {
		return nil, err
	}
	var msg dapMessage
	if err := json.Unmarshal(buf, &msg); err != nil {
		return nil, err
	}
	return msg, nil
}

func (c *dapConn) write(v interface{}) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	fmt.Fprintf(c.out, "Content-Length: %d\r\n\r\n", len(data))
	_, _ = c.out.Write(data)
}

func (c *dapConn) send(v dapMessage) {
	c.seq++
	v["seq"] = c.seq
	c.write(v)
}

func (c *dapConn) respond(req dapMessage, success bool, body interface{}, message string) {
	resp := dapMessage{
		"type": "response", "request_seq": req["seq"], "success": success,
		"command": req["command"],
	}
	if body != nil {
		resp["body"] = body
	}
	if message != "" {
		resp["message"] = message
	}
	c.send(resp)
}

func (c *dapConn) event(name string, body interface{}) {
	c.send(dapMessage{"type": "event", "event": name, "body": body})
}

func dapArgString(m dapMessage, key string) string {
	if args, ok := m["arguments"].(map[string]interface{}); ok {
		if v, ok := args[key].(string); ok {
			return v
		}
	}
	return ""
}

func dapArgs(m dapMessage) map[string]interface{} {
	if args, ok := m["arguments"].(map[string]interface{}); ok {
		return args
	}
	return map[string]interface{}{}
}

func dapArgInt(v interface{}, def int) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, err := n.Int64()
		if err == nil {
			return int(i)
		}
	}
	return def
}

// miSession is a small GDB/MI client. Commands carry numeric tokens; the
// reader dispatches result records to the waiting caller and turns async
// stop records into events.
type miSession struct {
	cmd      *exec.Cmd
	in       io.WriteCloser
	mu       sync.Mutex
	seq      int
	pending  map[string]chan string
	events   chan string
	done     chan struct{}
	closeOne sync.Once
}

func startMISession(binary string) (*miSession, error) {
	gdb, err := exec.LookPath("gdb")
	if err != nil {
		return nil, fmt.Errorf("gdb is required for ahoy dap: %w", err)
	}
	cmd := exec.Command(gdb, "--interpreter=mi2", "-q", binary)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	s := &miSession{
		cmd: cmd, in: stdin, pending: map[string]chan string{},
		events: make(chan string, 32), done: make(chan struct{}),
	}
	go s.readLoop(bufio.NewReader(stdout))
	_, _ = s.command("-gdb-set pagination off")
	_, _ = s.command("-gdb-set confirm off")
	_, _ = s.command("-gdb-set mi-async on")
	return s, nil
}

func (s *miSession) readLoop(r *bufio.Reader) {
	defer func() {
		s.closeOne.Do(func() { close(s.done) })
		close(s.events)
	}()
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" || line == "(gdb)" || strings.HasPrefix(line, "~") || strings.HasPrefix(line, "&") {
			continue
		}
		token := ""
		rest := line
		i := 0
		for i < len(line) && line[i] >= '0' && line[i] <= '9' {
			i++
		}
		if i > 0 && i < len(line) && (line[i] == '^' || line[i] == '*' || line[i] == '+') {
			token = line[:i]
			rest = line[i:]
		}
		if token != "" {
			s.mu.Lock()
			ch, ok := s.pending[token]
			if ok {
				delete(s.pending, token)
			}
			s.mu.Unlock()
			if ok {
				select {
				case ch <- line:
				default:
				}
				continue
			}
		}
		if strings.HasPrefix(rest, "*stopped") {
			select {
			case s.events <- line:
			default:
			}
			continue
		}
		if strings.HasPrefix(rest, "*exited") {
			select {
			case s.events <- line:
			default:
			}
		}
	}
}

func (s *miSession) command(cmd string) (string, error) {
	s.mu.Lock()
	s.seq++
	token := strconv.Itoa(s.seq)
	ch := make(chan string, 1)
	s.pending[token] = ch
	_, err := fmt.Fprintf(s.in, "%s%s\n", token, cmd)
	s.mu.Unlock()
	if err != nil {
		return "", err
	}
	select {
	case line := <-ch:
		if strings.Contains(line, "^error") {
			return line, fmt.Errorf("gdb: %s", line)
		}
		return line, nil
	case <-s.done:
		return "", fmt.Errorf("gdb exited")
	case <-time.After(8 * time.Second):
		s.mu.Lock()
		delete(s.pending, token)
		s.mu.Unlock()
		return "", fmt.Errorf("gdb timed out running %s", cmd)
	}
}

func (s *miSession) close() {
	s.closeOne.Do(func() { close(s.done) })
	_ = s.in.Close()
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	_, _ = s.cmd.Process.Wait()
}

func miQuote(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	s = strings.ReplaceAll(s, "\n", "\\n")
	return "\"" + s + "\""
}

func miUnescape(s string) string {
	s = strings.ReplaceAll(s, "\\n", "\n")
	s = strings.ReplaceAll(s, "\\t", "\t")
	s = strings.ReplaceAll(s, "\\\"", "\"")
	s = strings.ReplaceAll(s, "\\\\", "\\")
	return s
}

var (
	miFieldRe   = regexp.MustCompile(`([A-Za-z0-9_-]+)="((?:[^"\\]|\\.)*)"`)
	miFrameRe   = regexp.MustCompile(`(?:^|[,{])(?:frame|stack-args)?=?\{([^}]*)\}`)
	miBkptNoRe  = regexp.MustCompile(`bkpt=\{.*?number="([0-9]+)"`)
	miStoppedRe = regexp.MustCompile(`\*stopped,(.*)$`)
)

func miFields(segment string) map[string]string {
	out := map[string]string{}
	for _, m := range miFieldRe.FindAllStringSubmatch(segment, -1) {
		out[m[1]] = miUnescape(m[2])
	}
	return out
}

// miBraceSegments returns the contents of every `frame={...}` object,
// balancing nested braces (stack frames include args=[{name=...,value=...}]).
func miFrameSegments(line string) []string {
	var out []string
	for start := 0; ; {
		idx := strings.Index(line[start:], "frame={")
		if idx < 0 {
			break
		}
		open := start + idx + len("frame={")
		depth := 1
		inStr := false
		esc := false
		end := open
		for end < len(line) && depth > 0 {
			c := line[end]
			if inStr {
				if esc {
					esc = false
				} else if c == '\\' {
					esc = true
				} else if c == '"' {
					inStr = false
				}
			} else {
				switch c {
				case '"':
					inStr = true
				case '{':
					depth++
				case '}':
					depth--
				}
			}
			if depth == 0 {
				break
			}
			end++
		}
		if depth != 0 {
			break
		}
		out = append(out, line[open:end])
		start = end + 1
	}
	return out
}

func parseMIFrames(line string) []map[string]interface{} {
	var frames []map[string]interface{}
	for _, seg := range miFrameSegments(line) {
		f := miFields(seg)
		if f["level"] == "" {
			continue
		}
		lineNo, _ := strconv.Atoi(f["line"])
		level, _ := strconv.Atoi(f["level"])
		name := f["func"]
		if name == "" {
			name = "<unknown>"
		}
		frame := map[string]interface{}{
			"id": level + 1, "name": name, "line": lineNo, "column": 0,
		}
		if f["file"] != "" {
			frame["source"] = map[string]interface{}{
				"name": filepath.Base(f["file"]), "path": f["file"],
			}
		}
		frames = append(frames, frame)
	}
	return frames
}

func parseMIVariables(line string) []map[string]interface{} {
	var vars []map[string]interface{}
	seen := map[string]bool{}
	for _, m := range miFrameRe.FindAllStringSubmatch(line, -1) {
		f := miFields(m[1])
		name := f["name"]
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		vars = append(vars, map[string]interface{}{
			"name": name, "value": f["value"], "variablesReference": 0,
		})
	}
	// Plain `name="...",value="..."` entries (arguments) do not have braces.
	for _, m := range regexp.MustCompile(`\{name="((?:[^"\\]|\\.)*)",value="((?:[^"\\]|\\.)*)"\}`).FindAllStringSubmatch(line, -1) {
		name := miUnescape(m[1])
		if seen[name] {
			continue
		}
		seen[name] = true
		vars = append(vars, map[string]interface{}{
			"name": name, "value": miUnescape(m[2]), "variablesReference": 0,
		})
	}
	return vars
}

type dapState struct {
	conn          *dapConn
	exe           string
	sourceFile    string
	tmpDir        string
	binary        string
	gdb           *miSession
	breakpoints   map[string][]string // source path -> gdb breakpoint numbers
	pendingBP     map[string][]int
	started       bool
	exited        bool
	tmpDirOwned   bool
	stopOnEntry   bool
	lastStopLine  string
	lastStopEvent string
}

func (st *dapState) cleanup() {
	if st.gdb != nil {
		st.gdb.close()
		st.gdb = nil
	}
	if st.tmpDirOwned && st.tmpDir != "" {
		_ = os.RemoveAll(st.tmpDir)
		st.tmpDirOwned = false
	}
}

func (st *dapState) launchProgram(file string, tmpOut string) (string, error) {
	if file == "" {
		return "", fmt.Errorf("launch needs a .ahoy source file in arguments.program (or run `ahoy dap -f file`)")
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	if !strings.HasSuffix(strings.ToLower(abs), ".ahoy") {
		if info, err := os.Stat(abs); err == nil && !info.IsDir() {
			st.binary = abs
			return abs, nil
		}
		return "", fmt.Errorf("launch target %q is not an .ahoy file", file)
	}
	if tmpOut == "" {
		tmpOut, err = os.MkdirTemp("", "ahoy-dap-*")
		if err != nil {
			return "", err
		}
		st.tmpDirOwned = true
	}
	st.tmpDir = tmpOut
	bin := filepath.Join(tmpOut, "dapbin")
	compile := exec.Command(st.exe, "-f", abs, "-no-run", "-debug-info", "-quiet", "-output-dir", tmpOut, "-o", "dapbin")
	out, err := compile.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("compile failed: %s", strings.TrimSpace(string(out)))
	}
	st.binary = bin
	return bin, nil
}

func (st *dapState) applyBreakpoints(path string, lines []int) []map[string]interface{} {
	results := make([]map[string]interface{}, 0, len(lines))
	if st.gdb == nil {
		st.pendingBP[path] = append([]int(nil), lines...)
		for _, ln := range lines {
			results = append(results, map[string]interface{}{"verified": false, "line": ln})
		}
		return results
	}
	for _, old := range st.breakpoints[path] {
		_, _ = st.gdb.command("-break-delete " + old)
	}
	st.breakpoints[path] = nil
	for _, ln := range lines {
		line, err := st.gdb.command(fmt.Sprintf("-break-insert --source %s --line %d", miQuote(path), ln))
		bp := map[string]interface{}{"verified": err == nil, "line": ln}
		if err == nil {
			if m := miBkptNoRe.FindStringSubmatch(line); m != nil {
				st.breakpoints[path] = append(st.breakpoints[path], m[1])
				if n, err := strconv.Atoi(m[1]); err == nil {
					bp["id"] = n
				}
			}
		} else {
			bp["message"] = err.Error()
		}
		results = append(results, bp)
	}
	return results
}

func (st *dapState) startGDB() error {
	if st.gdb != nil {
		return nil
	}
	if st.binary == "" {
		return fmt.Errorf("no program launched")
	}
	g, err := startMISession(st.binary)
	if err != nil {
		return err
	}
	st.gdb = g
	// Apply breakpoints queued before launch completed.
	for path, lines := range st.pendingBP {
		st.applyBreakpoints(path, lines)
	}
	delete(st.pendingBP, "")
	return nil
}

func (st *dapState) handleStop(line string) []dapMessage {
	fields := miFields(line)
	reason := fields["reason"]
	switch {
	case strings.Contains(line, "exited"):
		st.exited = true
		code := 0
		if v := fields["exit-code"]; v != "" {
			code, _ = strconv.Atoi(v)
		}
		return []dapMessage{
			{"type": "event", "event": "exited", "body": map[string]interface{}{"exitCode": code}},
			{"type": "event", "event": "terminated", "body": map[string]interface{}{}},
		}
	}
	dapReason := "breakpoint"
	text := "breakpoint hit"
	switch reason {
	case "end-stepping-range", "function-finished", "location-reached":
		dapReason = "step"
		text = "step completed"
	case "signal-received":
		dapReason = "exception"
		text = "signal received"
	}
	return []dapMessage{{
		"type": "event", "event": "stopped",
		"body": map[string]interface{}{"reason": dapReason, "description": text, "threadId": 1, "allThreadsStopped": true},
	}}
}

func (st *dapState) handleRequest(req dapMessage) ([]dapMessage, bool) {
	cmd, _ := req["command"].(string)
	args := dapArgs(req)
	switch cmd {
	case "initialize":
		st.conn.respond(req, true, map[string]interface{}{
			"supportsConfigurationDoneRequest": true,
			"supportsFunctionBreakpoints":      false,
			"supportsConditionalBreakpoints":   false,
			"supportsEvaluateForHovers":        true,
			"supportsStepBack":                 false,
			"supportsSetVariable":              false,
			"supportsTerminateRequest":         true,
			"supportsRestartRequest":           false,
			"supportsExceptionInfoRequest":     false,
			"completionTriggerCharacters":      []string{"."},
		}, "")
		return []dapMessage{{"type": "event", "event": "initialized", "body": map[string]interface{}{}}}, false

	case "launch":
		file := ""
		if v, ok := args["program"].(string); ok {
			file = v
		} else if v, ok := args["file"].(string); ok {
			file = v
		}
		if file == "" {
			file = st.sourceFile
		}
		if v, ok := args["stopOnEntry"].(bool); ok {
			st.stopOnEntry = v
		}
		bin, err := st.launchProgram(file, "")
		if err != nil {
			st.conn.respond(req, false, nil, err.Error())
			return nil, false
		}
		if err := st.startGDB(); err != nil {
			st.conn.respond(req, false, nil, err.Error())
			return nil, false
		}
		st.conn.respond(req, true, nil, "")
		events := []dapMessage{
			{"type": "event", "event": "process", "body": map[string]interface{}{"name": filepath.Base(bin), "isLocalProcess": true, "startMethod": "launch"}},
		}
		// Process now comes from main's gdb.events select; see runDAPCommand.
		return events, false

	case "attach":
		st.conn.respond(req, false, nil, "attach is not supported; use launch")
		return nil, false

	case "setBreakpoints":
		source, _ := args["source"].(map[string]interface{})
		path, _ := source["path"].(string)
		if path != "" {
			if abs, err := filepath.Abs(path); err == nil {
				path = abs
			}
		}
		var lines []int
		if bps, ok := args["breakpoints"].([]interface{}); ok {
			for _, raw := range bps {
				if m, ok := raw.(map[string]interface{}); ok {
					lines = append(lines, dapArgInt(m["line"], 0))
				}
			}
		}
		result := st.applyBreakpoints(path, lines)
		st.conn.respond(req, true, map[string]interface{}{"breakpoints": result}, "")
		return nil, false

	case "setExceptionBreakpoints", "setFunctionBreakpoints":
		st.conn.respond(req, true, map[string]interface{}{"breakpoints": []interface{}{}}, "")
		return nil, false

	case "configurationDone":
		st.conn.respond(req, true, nil, "")
		if st.gdb == nil {
			return nil, false
		}
		if st.stopOnEntry && st.binary != "" {
			// Best-effort entry stop: break at the generated main symbol.
			if line, err := st.gdb.command("-break-insert ahoy_main"); err == nil {
				_ = line
			}
		}
		if _, err := st.gdb.command("-exec-run"); err != nil {
			st.conn.event("output", map[string]interface{}{"category": "stderr", "output": err.Error() + "\n"})
		}
		st.started = true
		return nil, false

	case "threads":
		st.conn.respond(req, true, map[string]interface{}{"threads": []interface{}{
			map[string]interface{}{"id": 1, "name": "main"},
		}}, "")
		return nil, false

	case "stackTrace":
		if st.gdb == nil {
			st.conn.respond(req, false, nil, "program is not running")
			return nil, false
		}
		line, err := st.gdb.command("-stack-list-frames")
		if err != nil {
			st.conn.respond(req, false, nil, err.Error())
			return nil, false
		}
		frames := parseMIFrames(line)
		st.conn.respond(req, true, map[string]interface{}{"stackFrames": frames, "totalFrames": len(frames)}, "")
		return nil, false

	case "scopes":
		st.conn.respond(req, true, map[string]interface{}{"scopes": []interface{}{
			map[string]interface{}{"name": "Locals", "variablesReference": 1001, "expensive": false},
		}}, "")
		return nil, false

	case "variables":
		if st.gdb == nil {
			st.conn.respond(req, false, nil, "program is not running")
			return nil, false
		}
		ref := dapArgInt(args["variablesReference"], 0)
		if ref != 1001 {
			st.conn.respond(req, true, map[string]interface{}{"variables": []interface{}{}}, "")
			return nil, false
		}
		line, err := st.gdb.command("-stack-list-variables --all-values")
		if err != nil {
			st.conn.respond(req, false, nil, err.Error())
			return nil, false
		}
		vars := parseMIVariables(line)
		st.conn.respond(req, true, map[string]interface{}{"variables": vars}, "")
		return nil, false

	case "frame":
		if st.gdb != nil {
			level := dapArgInt(args["frameId"], 1) - 1
			if level < 0 {
				level = 0
			}
			_, _ = st.gdb.command(fmt.Sprintf("-stack-select-frame %d", level))
		}
		st.conn.respond(req, true, nil, "")
		return nil, false

	case "continue":
		if st.gdb == nil {
			st.conn.respond(req, false, nil, "program is not running")
			return nil, false
		}
		if _, err := st.gdb.command("-exec-continue"); err != nil {
			st.conn.respond(req, false, nil, err.Error())
			return nil, false
		}
		st.conn.respond(req, true, map[string]interface{}{"allThreadsContinued": true}, "")
		return nil, false

	case "next", "stepIn", "stepOut":
		if st.gdb == nil {
			st.conn.respond(req, false, nil, "program is not running")
			return nil, false
		}
		miCmd := map[string]string{"next": "-exec-next", "stepIn": "-exec-step", "stepOut": "-exec-finish"}[cmd]
		if _, err := st.gdb.command(miCmd); err != nil {
			st.conn.respond(req, false, nil, err.Error())
			return nil, false
		}
		st.conn.respond(req, true, nil, "")
		return nil, false

	case "pause":
		if st.gdb != nil {
			_, _ = st.gdb.command("-exec-interrupt")
		}
		st.conn.respond(req, true, nil, "")
		return nil, false

	case "evaluate":
		expr, _ := args["expression"].(string)
		if st.gdb == nil || expr == "" {
			st.conn.respond(req, false, nil, "no stopped program or empty expression")
			return nil, false
		}
		line, err := st.gdb.command("-data-evaluate-expression " + miQuote(expr))
		if err != nil {
			st.conn.respond(req, false, nil, err.Error())
			return nil, false
		}
		value := ""
		if m := regexp.MustCompile(`value="((?:[^"\\]|\\.)*)"`).FindStringSubmatch(line); m != nil {
			value = miUnescape(m[1])
		}
		st.conn.respond(req, true, map[string]interface{}{"result": value, "variablesReference": 0}, "")
		return nil, false

	case "source":
		source, _ := args["source"].(map[string]interface{})
		path, _ := source["path"].(string)
		data, err := os.ReadFile(path)
		if err != nil {
			st.conn.respond(req, false, nil, err.Error())
			return nil, false
		}
		st.conn.respond(req, true, map[string]interface{}{"content": string(data), "mimeType": "text/x-ahoy"}, "")
		return nil, false

	case "disconnect", "terminate":
		st.conn.respond(req, true, nil, "")
		st.cleanup()
		return nil, true

	default:
		st.conn.respond(req, false, nil, "unsupported request: "+cmd)
		return nil, false
	}
}

func runDAPCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy dap", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	source := fs.String("f", "", "source .ahoy file used when launch omits program")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ahoy dap: %v\n", err)
		return 1
	}
	conn := &dapConn{in: bufio.NewReader(os.Stdin), out: os.Stdout}
	state := &dapState{conn: conn, exe: exe, sourceFile: *source, breakpoints: map[string][]string{}, pendingBP: map[string][]int{}}
	defer state.cleanup()

	reqCh := make(chan dapMessage)
	go func() {
		for {
			msg, err := conn.read()
			if err != nil {
				close(reqCh)
				return
			}
			reqCh <- msg
		}
	}()
	var gdbEvents <-chan string
	for {
		select {
		case req, ok := <-reqCh:
			if !ok {
				state.cleanup()
				return 0
			}
			events, quit := state.handleRequest(req)
			for _, ev := range events {
				conn.send(ev)
			}
			if state.gdb != nil && gdbEvents == nil {
				// The reader buffers async stop records, so events emitted
				// between launch and this select are not lost.
				gdbEvents = state.gdb.events
			}
			if quit {
				return 0
			}
		case line, ok := <-gdbEvents:
			if !ok {
				gdbEvents = nil
				continue
			}
			for _, ev := range state.handleStop(line) {
				conn.send(ev)
			}
		}
	}
}
