package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/shorttmp"
)

// scripts/c1-mcp.sh reads the shim's replies, so these tests run it against a
// stub shim that writes each reply in the literal shape director-mcp writes
// (json.Marshal sorts keys: {"content":[{"text":...,"type":"text"}]}, and an
// error adds "isError":true after the content). The stub never touches a bus.
const (
	c1StubOK    = `{"jsonrpc":"2.0","id":ID,"result":{"content":[{"text":"{\n  \"data\": \"Wait. The freeze lifts at 14:00.\"\n}","type":"text"}]}}`
	c1StubBusUp = `{"jsonrpc":"2.0","id":ID,"result":{"content":[{"text":"bus connecting (attempt 1, last error: none yet); the shim is still connecting to the bus, try again shortly","type":"text"}],"isError":true}}`
	c1StubErr   = `{"jsonrpc":"2.0","id":ID,"result":{"content":[{"text":"boom","type":"text"}],"isError":true}}`

	// The stub answers the first `fails` tools/call lines with the first file
	// and every later one with the second, and counts the calls it saw.
	c1StubShim = `#!/bin/sh
dir=$(dirname "$0")
n=0
while IFS= read -r line; do
  case "$line" in
  *'"method":"tools/call"'*)
    id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9]*\),.*/\1/')
    n=$((n + 1))
    echo "$n" >"$dir/calls"
    if [ "$n" -le "$(cat "$dir/fails")" ]; then f="$dir/first"; else f="$dir/then"; fi
    sed "s/ID/$id/" "$f"
    ;;
  esac
done
`
)

func runC1MCP(t *testing.T, fails, first, then string) (stdout, stderr string, code int, calls string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not on PATH")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "c1-mcp.sh"))
	if err != nil {
		t.Fatal(err)
	}
	root := shorttmp.Dir(t)
	bin := filepath.Join(root, "bin")
	home := filepath.Join(root, "h")
	for _, d := range []string{bin, home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{"fails": fails, "first": first + "\n", "then": then + "\n"}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "director-mcp"), []byte(c1StubShim), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, script, "alice", "wait_for_message", `{"max":1}`)
	cmd.Env = []string{
		"HOME=" + home, "TMPDIR=" + root, "PATH=" + bin + ":/usr/bin:/bin",
		"NATS_URL=nats://127.0.0.1:1", "DIRECTOR_TEAM=demo", "DIRECTOR_WORKSPACE=demo",
	}
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	if err := cmd.Run(); err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		code = ee.ExitCode()
	}
	c, _ := os.ReadFile(filepath.Join(bin, "calls"))
	return o.String(), e.String(), code, strings.TrimSpace(string(c))
}

const c1WantReply = "{\n  \"data\": \"Wait. The freeze lifts at 14:00.\"\n}\nshim exit: 0\n"

// A reply in the shim's literal shape prints as its text and the exit line, with
// none of the sorted-key tail left behind.
func TestC1MCPPrintsTheReplyTextWithNoTail(t *testing.T) {
	out, errOut, code, calls := runC1MCP(t, "0", c1StubOK, c1StubOK)
	if code != 0 || out != c1WantReply {
		t.Errorf("exit %d, stdout %q, stderr %q, want exit 0 and stdout %q", code, out, errOut, c1WantReply)
	}
	if strings.Contains(out, `"type"`) || strings.Contains(out, `\"`) {
		t.Errorf("stdout keeps part of the reply envelope or an escape: %q", out)
	}
	if calls != "1" {
		t.Errorf("the shim saw %s tool calls, want 1", calls)
	}
}

// The shim answers "bus connecting" until its bus is up; the helper sends the
// call again and prints only the real reply.
func TestC1MCPSendsTheCallAgainWhileTheBusIsConnecting(t *testing.T) {
	out, errOut, code, calls := runC1MCP(t, "2", c1StubBusUp, c1StubOK)
	if code != 0 || out != c1WantReply {
		t.Errorf("exit %d, stdout %q, stderr %q, want exit 0 and stdout %q", code, out, errOut, c1WantReply)
	}
	if calls != "3" {
		t.Errorf("the shim saw %s tool calls, want 3 (two answered bus connecting, then the real one)", calls)
	}
}

// An error reply other than "bus connecting" ends the run with its text and
// prints no transcript line.
func TestC1MCPStopsOnAnErrorReply(t *testing.T) {
	out, errOut, code, calls := runC1MCP(t, "0", c1StubErr, c1StubErr)
	if code == 0 {
		t.Errorf("exit 0 on an error reply; stdout %q", out)
	}
	if out != "" {
		t.Errorf("stdout %q, want nothing printed for an error reply", out)
	}
	if !strings.Contains(errOut, "the shim returned an error: boom") {
		t.Errorf("stderr %q does not carry the error text", errOut)
	}
	if calls != "1" {
		t.Errorf("the shim saw %s tool calls, want 1 (an error that is not bus connecting is not retried)", calls)
	}
}
