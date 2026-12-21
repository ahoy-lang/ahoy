package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 15.10: `ahoy repl` persists declarations across lines and auto-prints bare
// expressions.
func TestReplPersistentSessionE2E(t *testing.T) {
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(compiler, "repl")
	cmd.Stdin = strings.NewReader("x: int = 5\nx + 7\n:quit\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("repl failed: %v\n%s", err, out)
	}
	text := string(out)
	if !strings.Contains(text, "12") {
		t.Errorf("repl did not auto-print expression result:\n%s", text)
	}
	if !strings.Contains(text, "Ahoy REPL") {
		t.Errorf("repl banner missing:\n%s", text)
	}
}

// 15.8: `ahoy test` discovers a directory, runs each file and honours
// expect/expect-not directives.
func TestTestCommandRunnerE2E(t *testing.T) {
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	passFile := filepath.Join(dir, "ok_test.ahoy")
	if err := os.WriteFile(passFile, []byte("program ok_test\n? expect: PASS ok\n? expect-not: forbidden\n? expect-line: exact line\n@ main || do\n  print(\"PASS ok\")\n  print(\"exact line\")\n$\n"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(compiler, "test", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("ahoy test run failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "1 passed, 0 failed") {
		t.Errorf("expected 1 passed summary:\n%s", out)
	}
	badFile := filepath.Join(dir, "bad_test.ahoy")
	if err := os.WriteFile(badFile, []byte("program bad_test\n? expect: MISSING\n@ main || do\n  print(\"nope\")\n$\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(compiler, "test", dir)
	out, err = cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected failing test to exit nonzero:\n%s", out)
	}
	if !strings.Contains(string(out), "1 passed, 1 failed") {
		t.Errorf("expected mixed summary:\n%s", out)
	}
}

// --- minimal DAP client over stdio -----------------------------------------

type dapMsg map[string]interface{}

type dapClient struct {
	w   io.Writer
	r   *bufio.Reader
	seq int
}

func newDAPClient(w io.Writer, r io.Reader) *dapClient {
	return &dapClient{w: w, r: bufio.NewReader(r)}
}

func (c *dapClient) send(command string, args map[string]interface{}) int {
	c.seq++
	msg := map[string]interface{}{"seq": c.seq, "type": "request", "command": command}
	if args != nil {
		msg["arguments"] = args
	}
	body, _ := json.Marshal(msg)
	fmt.Fprintf(c.w, "Content-Length: %d\r\n\r\n", len(body))
	_, _ = c.w.Write(body)
	return c.seq
}

func (c *dapClient) readMessage() (dapMsg, error) {
	contentLen := -1
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "content-length:") {
			n, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(line, ":", 2)[1]))
			if err != nil {
				return nil, err
			}
			contentLen = n
		}
	}
	if contentLen < 0 {
		return nil, fmt.Errorf("DAP message missing Content-Length")
	}
	buf := make([]byte, contentLen)
	if _, err := io.ReadFull(c.r, buf); err != nil {
		return nil, err
	}
	var msg dapMsg
	if err := json.Unmarshal(buf, &msg); err != nil {
		return nil, err
	}
	return msg, nil
}

func readWithTimeout(c *dapClient, d time.Duration) (dapMsg, error) {
	type result struct {
		msg dapMsg
		err error
	}
	ch := make(chan result, 1)
	go func() {
		m, err := c.readMessage()
		ch <- result{m, err}
	}()
	select {
	case r := <-ch:
		return r.msg, r.err
	case <-time.After(d):
		return nil, fmt.Errorf("timeout waiting for DAP message")
	}
}

func (c *dapClient) waitResponse(reqSeq int, timeout time.Duration) (dapMsg, error) {
	deadline := time.Now().Add(timeout)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return nil, fmt.Errorf("timeout waiting for response to seq %d", reqSeq)
		}
		msg, err := readWithTimeout(c, left)
		if err != nil {
			return nil, err
		}
		if msg["type"] == "response" && int(msg["request_seq"].(float64)) == reqSeq {
			if success, _ := msg["success"].(bool); !success {
				return msg, fmt.Errorf("request %d failed: %v", reqSeq, msg["message"])
			}
			return msg, nil
		}
	}
}

func (c *dapClient) waitEvent(name string, timeout time.Duration) (dapMsg, error) {
	deadline := time.Now().Add(timeout)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return nil, fmt.Errorf("timeout waiting for event %s", name)
		}
		msg, err := readWithTimeout(c, left)
		if err != nil {
			return nil, err
		}
		if msg["type"] == "event" && msg["event"] == name {
			return msg, nil
		}
	}
}

// 15.10: `ahoy dap` speaks Debug Adapter Protocol over stdio: launch, set a
// breakpoint, stop, inspect stack/scopes/variables/evaluate, step and continue.
func TestDAPAdapterE2E(t *testing.T) {
	if _, err := exec.LookPath("gdb"); err != nil {
		t.Skip("gdb unavailable")
	}
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "dapdemo.ahoy")
	src := "program dapdemo\n@ main || do\n  x: int = 10\n  y: int = x + 5\n  print(y)\n$\n"
	if err := os.WriteFile(source, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(compiler, "dap")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()
	c := newDAPClient(stdin, stdout)

	seq := c.send("initialize", map[string]interface{}{"adapterID": "ahoy", "linesStartAt1": true})
	if _, err := c.waitResponse(seq, 15*time.Second); err != nil {
		t.Fatalf("initialize: %v (stderr: %s)", err, stderr.String())
	}
	seq = c.send("launch", map[string]interface{}{"program": source})
	if _, err := c.waitResponse(seq, 20*time.Second); err != nil {
		t.Fatalf("launch: %v (stderr: %s)", err, stderr.String())
	}
	seq = c.send("setBreakpoints", map[string]interface{}{
		"source":      map[string]interface{}{"path": source},
		"breakpoints": []map[string]interface{}{{"line": 4}},
	})
	if _, err := c.waitResponse(seq, 10*time.Second); err != nil {
		t.Fatalf("setBreakpoints: %v", err)
	}
	seq = c.send("configurationDone", nil)
	if _, err := c.waitResponse(seq, 10*time.Second); err != nil {
		t.Fatalf("configurationDone: %v", err)
	}
	if _, err := c.waitEvent("stopped", 30*time.Second); err != nil {
		t.Fatalf("breakpoint stop: %v (stderr: %s)", err, stderr.String())
	}

	seq = c.send("stackTrace", map[string]interface{}{"threadId": 1})
	resp, err := c.waitResponse(seq, 10*time.Second)
	if err != nil {
		t.Fatalf("stackTrace: %v", err)
	}
	body, _ := resp["body"].(map[string]interface{})
	frames, _ := body["stackFrames"].([]interface{})
	if len(frames) == 0 {
		t.Fatalf("stackTrace returned no frames: %v", resp)
	}
	frame, _ := frames[0].(map[string]interface{})
	frameID, _ := frame["id"].(float64)

	seq = c.send("scopes", map[string]interface{}{"frameId": int(frameID)})
	resp, err = c.waitResponse(seq, 10*time.Second)
	if err != nil {
		t.Fatalf("scopes: %v", err)
	}
	body, _ = resp["body"].(map[string]interface{})
	scopes, _ := body["scopes"].([]interface{})
	if len(scopes) == 0 {
		t.Fatalf("scopes returned none: %v", resp)
	}
	scope0, _ := scopes[0].(map[string]interface{})
	varRef, _ := scope0["variablesReference"].(float64)

	seq = c.send("variables", map[string]interface{}{"variablesReference": int(varRef)})
	resp, err = c.waitResponse(seq, 10*time.Second)
	if err != nil {
		t.Fatalf("variables: %v", err)
	}
	body, _ = resp["body"].(map[string]interface{})
	varList, _ := body["variables"].([]interface{})
	foundX := false
	for _, item := range varList {
		if m, ok := item.(map[string]interface{}); ok && m["name"] == "x" && strings.Contains(fmt.Sprint(m["value"]), "10") {
			foundX = true
		}
	}
	if !foundX {
		t.Fatalf("locals missing x=10: %v", varList)
	}

	seq = c.send("evaluate", map[string]interface{}{"expression": "x", "frameId": int(frameID)})
	resp, err = c.waitResponse(seq, 10*time.Second)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	body, _ = resp["body"].(map[string]interface{})
	if !strings.Contains(fmt.Sprint(body["result"]), "10") {
		t.Fatalf("evaluate x = %v", body["result"])
	}

	seq = c.send("next", map[string]interface{}{"threadId": 1})
	if _, err := c.waitResponse(seq, 10*time.Second); err != nil {
		t.Fatalf("next: %v", err)
	}
	if _, err := c.waitEvent("stopped", 15*time.Second); err != nil {
		t.Fatalf("step stop: %v", err)
	}
	seq = c.send("continue", map[string]interface{}{"threadId": 1})
	if _, err := c.waitResponse(seq, 10*time.Second); err != nil {
		t.Fatalf("continue: %v", err)
	}
	// Drain events until the process exits.
	deadline := time.Now().Add(20 * time.Second)
	exited := false
	for !exited && time.Now().Before(deadline) {
		msg, err := readWithTimeout(c, time.Until(deadline))
		if err != nil {
			break
		}
		if msg["type"] == "event" && (msg["event"] == "exited" || msg["event"] == "terminated") {
			exited = true
		}
	}
	if !exited {
		t.Fatalf("program did not exit after continue (stderr: %s)", stderr.String())
	}
	seq = c.send("disconnect", nil)
	if _, err := c.waitResponse(seq, 10*time.Second); err != nil {
		t.Errorf("disconnect: %v", err)
	}
	_ = stdin.Close()
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	select {
	case err := <-waitCh:
		if err != nil {
			t.Errorf("dap process exit: %v (stderr: %s)", err, stderr.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Errorf("dap process did not exit")
	}
}

// Imported packages/files from different directories can share a basename
// (e.g. engine/prefab.ahoy and a game's scripts/prefab.ahoy). Multi-TU
// splitting must not let one generated slug overwrite the other.
func TestSameBasenameImportsCompile(t *testing.T) {
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "engine"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "engine", "prefab.ahoy"), []byte("program libprefab\n@ engine_prefab || int do\n  return 1\n$\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "prefab.ahoy"), []byte("@ game_prefab || int do\n  return 2\n$\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mainSrc := "program slugtest\nimport \"engine\"\nimport \"scripts/prefab.ahoy\"\n@ main || do\n  print(engine_prefab())\n  print(game_prefab())\n$\n"
	if err := os.WriteFile(filepath.Join(dir, "main.ahoy"), []byte(mainSrc), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(compiler, "-f", "main.ahoy", "-r", "-quiet", "-output-dir", "out", "-o", "slugtest")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("compile/run with colliding basenames failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "1\n2\n") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}
