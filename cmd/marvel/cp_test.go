package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/shorttmp"
)

// cpDaemon is a stand-in daemon on a unix socket, named "lab" in the client
// config. It records each request and answers with reply; a nil reply means
// it reads the request and never answers.
type cpDaemon struct {
	mu   sync.Mutex
	reqs []daemonrpc.Request
}

func newCPDaemon(t *testing.T, reply func(daemonrpc.Request) any) *cpDaemon {
	t.Helper()
	t.Setenv("HOME", shorttmp.Dir(t))
	sock := filepath.Join(shorttmp.Dir(t), "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop); _ = l.Close() })
	d := &cpDaemon{}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				var req daemonrpc.Request
				if json.NewDecoder(c).Decode(&req) != nil {
					return
				}
				d.mu.Lock()
				d.reqs = append(d.reqs, req)
				d.mu.Unlock()
				if reply == nil {
					<-stop
					return
				}
				b, _ := json.Marshal(reply(req))
				_ = json.NewEncoder(c).Encode(daemonrpc.Response{Result: b})
			}()
		}
	}()
	layout, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(layout.Config()), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := "clusters:\n  - name: lab\n    socket: " + sock + "\n"
	if err := os.WriteFile(layout.Config(), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *cpDaemon) requests() []daemonrpc.Request {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]daemonrpc.Request(nil), d.reqs...)
}

func runCP(args ...string) (string, error) {
	cmd := newRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"cp"}, args...))
	err := cmd.Execute()
	text := out.String()
	if err != nil {
		text += err.Error()
	}
	return text, err
}

func cpSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func cpServes(content []byte, sum string) func(daemonrpc.Request) any {
	return func(daemonrpc.Request) any {
		return api.FileGetResult{Path: "a.txt", Bytes: int64(len(content)), SHA256: sum, Content: content}
	}
}

func wantFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Errorf("%s holds %q (%v), want %q", path, got, err, want)
	}
}

func wantOnly(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != strings.Join(names, ",") {
		t.Errorf("%s holds %v, want %v", dir, got, names)
	}
}

// O3: a pull never replaces an existing file unless --replace is given.
func TestCpPullDoesNotClobberWithoutReplace(t *testing.T) {
	content := []byte("from the daemon\n")
	newCPDaemon(t, cpServes(content, cpSum(content)))
	dir := t.TempDir()
	dst := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(dst, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runCP("lab:a.txt", dst)
	if err == nil || !strings.Contains(out, "--replace") {
		t.Errorf("a pull onto an existing file: err = %v, output %q; want a refusal that names --replace", err, out)
	}
	wantFile(t, dst, "mine\n")
	wantOnly(t, dir, "a.txt")

	out, err = runCP("--replace", "lab:a.txt", dst)
	if err != nil {
		t.Fatalf("a pull with --replace: %v\n%s", err, out)
	}
	wantFile(t, dst, string(content))
	wantOnly(t, dir, "a.txt")

	// A new name is placed, and the client prints its audit line (U3).
	fresh := filepath.Join(dir, "b.txt")
	out, err = runCP("lab:a.txt", fresh)
	if err != nil {
		t.Fatalf("a pull to a new name: %v\n%s", err, out)
	}
	wantFile(t, fresh, string(content))
	wantOnly(t, dir, "a.txt", "b.txt")
	for _, want := range []string{`"outcome":"read"`, cpSum(content), `"path":"a.txt"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the client's audit line lacks %s:\n%s", want, out)
		}
	}
}

// I2: the client checks the daemon's digest before it places the file.
func TestCpPullRefusesADigestMismatch(t *testing.T) {
	newCPDaemon(t, cpServes([]byte("altered"), cpSum([]byte("as read"))))
	dir := t.TempDir()
	out, err := runCP("lab:a.txt", filepath.Join(dir, "a.txt"))
	if err == nil || !strings.Contains(out, "sha256") {
		t.Errorf("a reply whose digest does not match: err = %v, output %q; want a refusal that names the sha256", err, out)
	}
	wantOnly(t, dir)
}

// A push sends the bytes, their size and digest, the workspace and whether it
// may replace (I1).
func TestCpPushSendsTheFileAndItsDigest(t *testing.T) {
	content := []byte("to the daemon\n")
	d := newCPDaemon(t, func(daemonrpc.Request) any {
		return api.FilePutResult{Path: "in/a.txt", Bytes: int64(len(content)), SHA256: cpSum(content)}
	})
	src := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(src, content, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runCP("--workspace", "ws1", src, "lab:in/a.txt")
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	reqs := d.requests()
	if len(reqs) != 1 || reqs[0].Method != daemonrpc.MethodFilePut {
		t.Fatalf("the daemon got %+v, want one file.put", reqs)
	}
	var got api.FilePutRequest
	if err := json.Unmarshal(reqs[0].Params, &got); err != nil {
		t.Fatal(err)
	}
	if got.Workspace != "ws1" || got.Path != "in/a.txt" || got.Replace ||
		got.Size != int64(len(content)) || got.SHA256 != cpSum(content) || !bytes.Equal(got.Content, content) {
		t.Errorf("file.put params = %+v", got)
	}
	if !strings.Contains(out, `"outcome":"written"`) {
		t.Errorf("the client's audit line does not say written:\n%s", out)
	}
}

// A7: a timeout on the exchange is reported as unknown, not as a refusal: the
// daemon may still place the file. "no answer within" is the client's own
// wording for a timeout.
func TestCpReportsATimeoutAsUnknown(t *testing.T) {
	d := newCPDaemon(t, nil)
	src := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "got.txt")
	for _, args := range [][]string{
		{"--timeout", "300ms", src, "lab:a.txt"},
		{"--timeout", "300ms", "lab:a.txt", dst},
	} {
		out, err := runCP(args...)
		if err == nil || !strings.Contains(out, "unknown") || !strings.Contains(out, "no answer within") ||
			strings.Contains(out, "refused:") {
			t.Errorf("cp %v with no answer: err = %v, output %q; want it reported as unknown", args, err, out)
		}
	}
	if n := len(d.requests()); n != 2 {
		t.Errorf("the daemon got %d requests, want 2", n)
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Errorf("a pull that timed out left %s behind (%v)", dst, err)
	}
}
