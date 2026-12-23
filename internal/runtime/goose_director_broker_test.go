package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	njs "github.com/nats-io/nats.go/jetstream"
	"gopkg.in/yaml.v3"

	"github.com/arcavenae/marvel/internal/api"
)

// Both are read at package start: the test guard removes DIRECTOR_* before the
// tests run.
var (
	gooseDirectorMCPBin = os.Getenv("DIRECTOR_MCP_BIN")
	gooseDirectorCIRun  = os.Getenv("CI") != ""
)

// A goose seat's seeded entry and launch env are enough to start director-mcp
// against a scratch broker, list the seat in the roster and receive a message.
// goose itself is not run: the test starts the command config.yaml names.
func TestGooseSeededDirectorReachesAScratchBroker(t *testing.T) {
	if gooseDirectorMCPBin == "" {
		t.Skip("DIRECTOR_MCP_BIN not set")
	}
	url := gooseScratchBroker(t)
	ctx := gooseContext(t, func(rt *api.Runtime) {
		rt.Goose = &api.GooseRuntime{Posture: api.GoosePostureAuto, DirectorCommand: gooseDirectorMCPBin}
	})
	ctx.BusURL = url
	res, err := (&Goose{}).Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	spec, _ := (&Goose{}).SessionHome(ctx)
	if err := spec.Seed(ctx.HarnessHomePath); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	var cfg struct {
		Extensions map[string]struct {
			Cmd  string   `yaml:"cmd"`
			Args []string `yaml:"args"`
		} `yaml:"extensions"`
	}
	if err := yaml.Unmarshal(readFile(t, filepath.Join(ctx.HarnessHomePath, "config", "config.yaml")), &cfg); err != nil {
		t.Fatalf("config.yaml: %v", err)
	}
	entry, ok := cfg.Extensions["director"]
	if !ok {
		t.Fatal("config.yaml carries no director extension")
	}

	env := func(over map[string]string) []string {
		out := []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir()}
		for k, v := range res.Env {
			if _, replaced := over[k]; !replaced {
				out = append(out, k+"="+v)
			}
		}
		for k, v := range over {
			out = append(out, k+"="+v)
		}
		return out
	}
	seat := startMCP(t, entry.Cmd, entry.Args, env(nil))
	peer := startMCP(t, entry.Cmd, entry.Args, env(map[string]string{"DIRECTOR_AGENT_ID": "squad-peer-g1-0"}))

	// The server connects to the bus after it starts answering, so both seats
	// appear in the roster some time later.
	var roster string
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		roster = peer.request(t, "tools/call", map[string]any{"name": "list_roster", "arguments": map[string]any{}})
		if strings.Contains(roster, ctx.Session.Name) && strings.Contains(roster, "squad-peer-g1-0") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("roster does not list the goose seat %s: %s", ctx.Session.Name, roster)
		}
	}
	const body = "hello goose seat"
	peer.call(t, "send_message", map[string]any{
		"to":           "agent://" + ctx.Team.Name + "/" + ctx.Session.Name,
		"workspace":    ctx.Workspace.Name,
		"performative": "INFORM",
		"text":         body,
	})
	if got := seat.call(t, "wait_for_message", map[string]any{"timeout_seconds": 20}); !strings.Contains(got, body) {
		t.Errorf("wait_for_message did not return the sent message: %s", got)
	}
}

// gooseScratchBroker starts a JetStream server on a free localhost port with the
// stream and presence buckets director's shim reads.
func gooseScratchBroker(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		if gooseDirectorCIRun {
			t.Fatal("nats-server not on PATH under CI")
		}
		t.Skip("nats-server not on PATH")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	conf := filepath.Join(t.TempDir(), "nats.conf")
	body := fmt.Sprintf("host: 127.0.0.1\nport: %d\njetstream {\n  store_dir: %q\n}\n", port, t.TempDir())
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-c", conf)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start nats-server: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	url := fmt.Sprintf("nats://127.0.0.1:%d", port)
	var nc *nats.Conn
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if nc, err = nats.Connect(url); err == nil {
			break
		}
	}
	if nc == nil {
		t.Fatalf("nats-server did not come up: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := njs.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := js.CreateStream(ctx, njs.StreamConfig{Name: "AGENT_INBOX", Subjects: []string{"agent.>"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(ctx, njs.KeyValueConfig{Bucket: "AGENT_STATE"}); err != nil {
		t.Fatal(err)
	}
	return url
}

// mcpProc is one director-mcp process spoken to over stdio, one JSON-RPC
// message per line.
type mcpProc struct {
	in    io.Writer
	lines chan []byte
	next  int
}

func startMCP(t *testing.T, bin string, args, env []string) *mcpProc {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", bin, err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	p := &mcpProc{in: in, lines: make(chan []byte, 64)}
	go func() {
		defer close(p.lines)
		s := bufio.NewScanner(out)
		s.Buffer(make([]byte, 1<<20), 1<<20)
		for s.Scan() {
			p.lines <- append([]byte(nil), s.Bytes()...)
		}
	}()
	p.request(t, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "marvel-test", "version": "0"},
	})
	p.write(t, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	return p
}

func (p *mcpProc) write(t *testing.T, msg map[string]any) {
	t.Helper()
	b, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.in.Write(append(b, '\n')); err != nil {
		t.Fatalf("write to director-mcp: %v", err)
	}
}

// request sends one request and returns the raw response carrying its id.
func (p *mcpProc) request(t *testing.T, method string, params map[string]any) string {
	t.Helper()
	p.next++
	id := p.next
	p.write(t, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	deadline := time.After(30 * time.Second)
	for {
		select {
		case line, ok := <-p.lines:
			if !ok {
				t.Fatalf("director-mcp closed stdout before answering %s", method)
			}
			var head struct {
				ID    any             `json:"id"`
				Error json.RawMessage `json:"error"`
			}
			if json.Unmarshal(line, &head) != nil || fmt.Sprint(head.ID) != fmt.Sprint(id) {
				continue
			}
			if head.Error != nil {
				t.Fatalf("%s: %s", method, head.Error)
			}
			return string(line)
		case <-deadline:
			t.Fatalf("no answer to %s", method)
		}
	}
}

func (p *mcpProc) call(t *testing.T, tool string, args map[string]any) string {
	t.Helper()
	res := p.request(t, "tools/call", map[string]any{"name": tool, "arguments": args})
	if strings.Contains(res, `"isError":true`) {
		t.Fatalf("%s failed: %s", tool, res)
	}
	return res
}
