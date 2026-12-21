package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/shorttmp"
)

// cpHangUp is a reply that closes the connection and sends nothing.
type cpHangUp struct{}

// cpRaw is a reply sent byte for byte, whether or not it is a Response.
type cpRaw []byte

// cpDaemon is a stand-in daemon on a unix socket, named "lab" in the client
// config. It records each request and answers with reply; a nil reply means
// it reads the request and never answers. A reply that is a
// daemonrpc.Response is sent as it is, so a test can answer with a refusal.
type cpDaemon struct {
	mu   sync.Mutex
	reqs []daemonrpc.Request
}

func newCPDaemon(t *testing.T, reply func(daemonrpc.Request) any) *cpDaemon {
	t.Helper()
	home := shorttmp.Dir(t)
	t.Setenv("HOME", home)
	// paths.Default prefers MARVEL_HOME, so it is pinned too.
	t.Setenv("MARVEL_HOME", filepath.Join(home, ".marvel"))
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
				answer := reply(req)
				if _, ok := answer.(cpHangUp); ok {
					return
				}
				if raw, ok := answer.(cpRaw); ok {
					_, _ = c.Write(raw)
					return
				}
				if resp, ok := answer.(daemonrpc.Response); ok {
					_ = json.NewEncoder(c).Encode(resp)
					return
				}
				b, _ := json.Marshal(answer)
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

// The fixture writes a client config, so it must not write one under a marvel
// home it was handed.
func TestCpFixtureLeavesAMarvelHomeAlone(t *testing.T) {
	handed := t.TempDir()
	t.Setenv("MARVEL_HOME", handed)
	newCPDaemon(t, nil)
	if _, err := os.Lstat(paths.WithHome(handed).Config()); !os.IsNotExist(err) {
		t.Errorf("the fixture wrote a config under the MARVEL_HOME it was handed (%v)", err)
	}
}

// U1, U3, U4: the client's line for a refusal names the daemon's rule, and on a
// K1 name it carries no digest, whatever rule refused, since that would
// fingerprint a credential. A2 and A3 run before the daemon checks the name.
func TestCpRefusalLineNamesTheRuleAndKeepsNoK1Digest(t *testing.T) {
	content := []byte("a private key\n")
	for _, tc := range []struct {
		name, rule, remote string
		digest             bool
	}{
		{"K1 rule", "K1", "lab:id_ed25519", false},
		{"A2 on a K1 name", "A2", "lab:id_ed25519", false},
		{"A3 on a K1 name", "A3", "lab:id_ed25519", false},
		{"A4 on a K1 name", "A4", "lab:id_ed25519", false},
		{"A8 on a K1 name", "A8", "lab:id_ed25519", false},
		{"K1 name in another case", "A3", "lab:AUTH.JSON", false},
		{"K1 parent directory", "A3", "lab:Credentials/token", false},
		{"A3 on another name", "A3", "lab:notes.txt", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newCPDaemon(t, func(daemonrpc.Request) any {
				return daemonrpc.Response{Error: "refused: " + tc.rule + " (a detail)"}
			})
			out, err := runCP(cpSource(t, "a.txt", content), tc.remote)
			if err == nil {
				t.Fatalf("a refused push succeeded:\n%s", out)
			}
			if !strings.Contains(out, `"outcome":"refused"`) || !strings.Contains(out, `"rule":"`+tc.rule+`"`) {
				t.Errorf("the client's line does not name the rule:\n%s", out)
			}
			if got := strings.Contains(out, cpSum(content)); got != tc.digest {
				t.Errorf("the client's output holds the digest = %v, want %v:\n%s", got, tc.digest, out)
			}
		})
	}
}

func cpSource(t *testing.T, name string, content []byte) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(src, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return src
}

func cpPutAnswers(sum string, size int) func(daemonrpc.Request) any {
	return func(daemonrpc.Request) any {
		return api.FilePutResult{Bytes: int64(size), SHA256: sum}
	}
}

// U1: a push that times out after the request was sent has no rule to go by,
// so the client reads K1 from the name.
func TestCpK1PushThatTimesOutPrintsNoDigest(t *testing.T) {
	content := []byte("a private key\n")
	newCPDaemon(t, nil)
	out, err := runCP(cpSource(t, "a.txt", content), "lab:auth.json", "--timeout", "300ms")
	if err == nil {
		t.Fatalf("an unanswered push succeeded:\n%s", out)
	}
	if !strings.Contains(out, `"outcome":"unknown"`) {
		t.Fatalf("no unknown line for a push that timed out:\n%s", out)
	}
	if strings.Contains(out, cpSum(content)) {
		t.Errorf("the client's output holds the digest of a K1 file:\n%s", out)
	}
}

// U1: the local name counts too, since its digest is the one printed.
func TestCpPushOfAK1LocalFilePrintsNoDigest(t *testing.T) {
	content := []byte("a token\n")
	newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
	out, err := runCP(cpSource(t, "auth.json", content), "lab:notes.txt")
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"outcome":"written"`) {
		t.Fatalf("no written line:\n%s", out)
	}
	if strings.Contains(out, cpSum(content)) {
		t.Errorf("the client's output holds the digest of a K1 file:\n%s", out)
	}
}

// U1: a local K1 name counts on every outcome, not on success alone.
func TestCpPushOfAK1LocalFileThatFailsPrintsNoDigest(t *testing.T) {
	content := []byte("a token\n")
	for name, tc := range map[string]struct {
		reply   func(daemonrpc.Request) any
		outcome string
	}{
		"refused": {func(daemonrpc.Request) any {
			return daemonrpc.Response{Error: "refused: A3 (a detail)"}
		}, "refused"},
		"timed out": {nil, "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			newCPDaemon(t, tc.reply)
			out, err := runCP(cpSource(t, "auth.json", content), "lab:notes.txt", "--timeout", "300ms")
			if err == nil {
				t.Fatalf("the push succeeded:\n%s", out)
			}
			if !strings.Contains(out, `"outcome":"`+tc.outcome+`"`) {
				t.Fatalf("no %s line:\n%s", tc.outcome, out)
			}
			if strings.Contains(out, cpSum(content)) {
				t.Errorf("the client's output holds the digest of a K1 file:\n%s", out)
			}
		})
	}
}

// U1: a pull carries no digest either, when the local name or the remote one is
// a K1 name.
func TestCpPullOfAK1NamePrintsNoDigest(t *testing.T) {
	content := []byte("from the daemon\n")
	other := cpSum([]byte("as read"))
	for name, tc := range map[string]struct {
		remote, local, sum, outcome string
	}{
		"into a K1 local name":     {"lab:notes.txt", "auth.json", cpSum(content), "read"},
		"mismatch, K1 remote name": {"lab:id_ed25519", "a.txt", other, "failed"},
		"mismatch, K1 local name":  {"lab:notes.txt", ".env", other, "failed"},
		"served under a K1 name":   {"lab:id_ed25519", "a.txt", cpSum(content), "read"},
	} {
		t.Run(name, func(t *testing.T) {
			newCPDaemon(t, cpServes(content, tc.sum))
			out, _ := runCP(tc.remote, filepath.Join(t.TempDir(), tc.local))
			if !strings.Contains(out, `"outcome":"`+tc.outcome+`"`) {
				t.Fatalf("no %s line:\n%s", tc.outcome, out)
			}
			if strings.Contains(out, cpSum(content)) || strings.Contains(out, tc.sum) {
				t.Errorf("the client's output holds a digest of a K1 file:\n%s", out)
			}
		})
	}
}

// U1: a push reads through a local link, so the file the link resolves to is
// named too, and a link with an ordinary name prints no digest of a K1 file.
func TestCpPushThroughALinkToAK1FilePrintsNoDigest(t *testing.T) {
	content := []byte("a private key\n")
	// The subtest name goes into t.TempDir, so it must not be a K1 name itself.
	for label, target := range map[string]string{
		"auth file":        "auth.json",
		"private key":      "id_ed25519",
		"parent directory": "credentials/token",
	} {
		for _, tc := range []struct {
			name, outcome string
			reply         func(daemonrpc.Request) any
		}{
			{"written", "written", cpPutAnswers(cpSum(content), len(content))},
			{"refused", "refused", func(daemonrpc.Request) any {
				return daemonrpc.Response{Error: "refused: A3 (a detail)"}
			}},
			{"timed out", "unknown", nil},
		} {
			t.Run(label+" "+tc.name, func(t *testing.T) {
				newCPDaemon(t, tc.reply)
				out, _ := runCP(cpLink(t, target, content), "lab:copy.txt", "--timeout", "300ms")
				if !strings.Contains(out, `"outcome":"`+tc.outcome+`"`) {
					t.Fatalf("no %s line:\n%s", tc.outcome, out)
				}
				if strings.Contains(out, cpSum(content)) {
					t.Errorf("the client's output holds the digest of the K1 file a link points to:\n%s", out)
				}
			})
		}
	}
}

// A link to an ordinary file keeps its digest.
func TestCpPushThroughALinkToAnOrdinaryFileKeepsItsDigest(t *testing.T) {
	content := []byte("some notes\n")
	newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
	out, err := runCP(cpLink(t, "plain.txt", content), "lab:copy.txt")
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if !strings.Contains(out, cpSum(content)) {
		t.Errorf("the client's line lost the digest of an ordinary file:\n%s", out)
	}
}

// cpLink writes content to target under a new directory and returns a link
// named notes.txt there that points to it.
func cpLink(t *testing.T, target string, content []byte) string {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, filepath.FromSlash(target))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, content, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "notes.txt")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// U3: a daemon error that is not a refusal does not say whether the work was
// done, and one of them says it may have been, so the client records unknown.
func TestCpDaemonErrorThatIsNotARefusalPrintsAnUnknownLine(t *testing.T) {
	const reply = "the file was placed and its directory could not be synced; the call may have landed"
	content := []byte("to the daemon\n")
	for _, tc := range []struct {
		name, direction, remote string
		push, digest            bool
	}{
		{"push", "put", "lab:a.txt", true, true},
		{"push of a K1 name", "put", "lab:auth.json", true, false},
		{"pull", "get", "lab:a.txt", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newCPDaemon(t, func(daemonrpc.Request) any { return daemonrpc.Response{Error: reply} })
			args := []string{tc.remote, filepath.Join(t.TempDir(), "a.txt")}
			if tc.push {
				args = []string{cpSource(t, "a.txt", content), tc.remote}
			}
			out, err := runCP(args...)
			if err == nil || !strings.Contains(err.Error(), reply) {
				t.Fatalf("err = %v, want the daemon's answer:\n%s", err, out)
			}
			if !strings.Contains(out, `"direction":"`+tc.direction+`"`) || !strings.Contains(out, `"outcome":"unknown"`) {
				t.Fatalf("no unknown line for a daemon error that is not a refusal:\n%s", out)
			}
			if got := strings.Contains(out, cpSum(content)); got != tc.digest {
				t.Errorf("the client's output holds the digest = %v, want %v:\n%s", got, tc.digest, out)
			}
		})
	}
}

// U1: the link may be a chain, sit in a parent directory, or name its target
// relatively. The subtest names go into t.TempDir, so none is a K1 name.
func TestCpPushThroughAnyShapeOfLinkToAK1FilePrintsNoDigest(t *testing.T) {
	content := []byte("a private key\n")
	for label, source := range map[string]func(t *testing.T, dir string) string{
		"chain of two": func(t *testing.T, dir string) string {
			cpWrite(t, filepath.Join(dir, "auth.json"), content)
			cpSymlink(t, filepath.Join(dir, "auth.json"), filepath.Join(dir, "first.txt"))
			cpSymlink(t, filepath.Join(dir, "first.txt"), filepath.Join(dir, "notes.txt"))
			return filepath.Join(dir, "notes.txt")
		},
		"linked parent": func(t *testing.T, dir string) string {
			cpWrite(t, filepath.Join(dir, "credentials", "token"), content)
			cpSymlink(t, filepath.Join(dir, "credentials"), filepath.Join(dir, "dl"))
			return filepath.Join(dir, "dl", "token")
		},
		"relative": func(t *testing.T, dir string) string {
			cpWrite(t, filepath.Join(dir, "auth.json"), content)
			cpSymlink(t, "auth.json", filepath.Join(dir, "notes.txt"))
			return filepath.Join(dir, "notes.txt")
		},
	} {
		t.Run(label, func(t *testing.T) {
			newCPDaemon(t, cpPutAnswers(cpSum(content), len(content)))
			out, err := runCP(source(t, t.TempDir()), "lab:copy.txt")
			if err != nil {
				t.Fatalf("push: %v\n%s", err, out)
			}
			if !strings.Contains(out, `"outcome":"written"`) {
				t.Fatalf("no written line:\n%s", out)
			}
			if strings.Contains(out, cpSum(content)) {
				t.Errorf("the client's output holds the digest of the K1 file a link points to:\n%s", out)
			}
		})
	}
}

// U1: a link source keeps its digest out on the other outcomes too.
func TestCpPushThroughALinkPrintsNoDigestOnOtherOutcomes(t *testing.T) {
	content := []byte("a private key\n")
	other := cpSum([]byte("as written"))
	for _, tc := range []struct {
		name, outcome string
		reply         any
	}{
		{"replaced", "replaced", api.FilePutResult{Bytes: int64(len(content)), SHA256: cpSum(content), Replaced: true}},
		{"mismatched reply", "failed", api.FilePutResult{Bytes: int64(len(content)), SHA256: other}},
		{"other daemon error", "unknown", daemonrpc.Response{Error: "the file was placed; the call may have landed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newCPDaemon(t, func(daemonrpc.Request) any {
				if resp, ok := tc.reply.(daemonrpc.Response); ok {
					return resp
				}
				return tc.reply
			})
			out, _ := runCP(cpLink(t, "auth.json", content), "lab:copy.txt", "--replace")
			if !strings.Contains(out, `"outcome":"`+tc.outcome+`"`) {
				t.Fatalf("no %s line:\n%s", tc.outcome, out)
			}
			if strings.Contains(out, cpSum(content)) || strings.Contains(out, other) {
				t.Errorf("the client's output holds a digest for a link to a K1 file:\n%s", out)
			}
		})
	}
}

// U3: an error raised before anything is sent has no client line.
func TestCpErrorBeforeTheSendPrintsNoLine(t *testing.T) {
	for _, tc := range []struct {
		name, config, remote, want string
	}{
		{"unknown cluster", "", "absent:a.txt", "absent"},
		{"bare TCP", "clusters:\n  - name: lab\n    server: 127.0.0.1:9\n", "lab:a.txt", "bare TCP"},
		{"no identity", "clusters:\n  - name: lab\n    server: ssh://nobody@127.0.0.1:9\n", "lab:a.txt", "explicit identity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newCPDaemon(t, nil)
			if tc.config != "" {
				layout, err := paths.Default()
				if err != nil {
					t.Fatal(err)
				}
				cpWrite(t, layout.Config(), []byte(tc.config))
			}
			out, err := runCP(cpSource(t, "a.txt", []byte("x")), tc.remote)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q:\n%s", err, tc.want, out)
			}
			if strings.Contains(out, `"outcome":`) {
				t.Errorf("a request that was never sent printed a client line:\n%s", out)
			}
		})
	}
}

func cpWrite(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

func cpSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// U3: a put reply with another digest still has a client line, and on a K1
// name neither digest is printed.
func TestCpPushWithAMismatchedReplyPrintsItsLine(t *testing.T) {
	content := []byte("to the daemon\n")
	other := cpSum([]byte("as written"))
	for _, tc := range []struct {
		name, local, remote string
		digest              bool
	}{
		{"other name", "a.txt", "lab:a.txt", true},
		{"K1 name", "a.txt", "lab:id_ed25519", false},
		{"K1 local name", "auth.json", "lab:notes.txt", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newCPDaemon(t, cpPutAnswers(other, len(content)))
			out, err := runCP(cpSource(t, tc.local, content), tc.remote)
			if err == nil {
				t.Fatalf("a mismatched reply succeeded:\n%s", out)
			}
			if !strings.Contains(out, `"outcome":"failed"`) {
				t.Errorf("no client line for a mismatched put reply:\n%s", out)
			}
			if got := strings.Contains(out, other); got != tc.digest {
				t.Errorf("the output holds the daemon's digest = %v, want %v:\n%s", got, tc.digest, out)
			}
			if !tc.digest && strings.Contains(out, cpSum(content)) {
				t.Errorf("the output holds the digest of a K1 file:\n%s", out)
			}
		})
	}
}

// U3: a failure after the request went out leaves the outcome unknown, however
// the exchange failed.
func TestCpSendThatFailsAfterTheRequestIsUnknown(t *testing.T) {
	for name, tc := range map[string]struct {
		reply any
		size  int
	}{
		"closed without a reply":        {cpHangUp{}, 16},
		"a result that does not decode": {"not a result", 16},
		"a reply that is not JSON":      {cpRaw("garbage\n"), 16},
		"a truncated reply":             {cpRaw(`{"result":`), 16},
		"a reply over the bound": {cpRaw(`{"result":"` +
			strings.Repeat("a", int(daemonrpc.MaxReplyBytes()))), 16},
	} {
		t.Run(name, func(t *testing.T) {
			newCPDaemon(t, func(daemonrpc.Request) any { return tc.reply })
			out, err := runCP(cpSource(t, "a.txt", make([]byte, tc.size)), "lab:a.txt")
			if err == nil {
				t.Fatalf("an unanswered push succeeded:\n%s", out)
			}
			if !strings.Contains(out, `"outcome":"unknown"`) {
				t.Errorf("no unknown line:\n%s", out)
			}
		})
	}
}

// A pull is sent too, and the daemon records a read it may have served.
func TestCpPullThatFailsAfterTheRequestIsUnknown(t *testing.T) {
	newCPDaemon(t, func(daemonrpc.Request) any { return cpHangUp{} })
	out, err := runCP("lab:a.txt", filepath.Join(t.TempDir(), "a.txt"))
	if err == nil {
		t.Fatalf("an unanswered pull succeeded:\n%s", out)
	}
	if !strings.Contains(out, `"outcome":"unknown"`) {
		t.Errorf("no unknown line:\n%s", out)
	}
}

// The write itself can fail, when the daemon closes before it has read the
// request. Some of it may have arrived.
func TestCpRequestThatCannotBeWrittenIsUnknown(t *testing.T) {
	newCPDaemon(t, nil)
	sock := filepath.Join(shorttmp.Dir(t), "c.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	layout, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	cfg := "clusters:\n  - name: lab\n    socket: " + sock + "\n"
	if err := os.WriteFile(layout.Config(), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	// Larger than a socket buffer, so the write cannot finish.
	out, err := runCP(cpSource(t, "a.txt", make([]byte, 4<<20)), "lab:a.txt")
	if err == nil || !strings.Contains(out, "send request") {
		t.Fatalf("err = %v, want a failed send:\n%s", err, out)
	}
	if !strings.Contains(out, `"outcome":"unknown"`) {
		t.Errorf("no unknown line:\n%s", out)
	}
}

// The other side of it: a daemon that is not there was sent nothing.
func TestCpSendThatNeverConnectsPrintsNoUnknownLine(t *testing.T) {
	newCPDaemon(t, nil)
	layout, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	cfg := "clusters:\n  - name: lab\n    socket: " + filepath.Join(shorttmp.Dir(t), "absent.sock") + "\n"
	if err := os.WriteFile(layout.Config(), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runCP(cpSource(t, "a.txt", []byte("x")), "lab:a.txt")
	if err == nil || !strings.Contains(out, "connect to daemon") || !strings.Contains(out, "absent.sock") {
		t.Fatalf("err = %v, want the failure to connect:\n%s", err, out)
	}
	if strings.Contains(out, `"outcome":`) {
		t.Errorf("a request that was never sent printed a client line:\n%s", out)
	}
}

// The help says which transports are refused.
func TestCpHelpNamesTheBareTCPRefusal(t *testing.T) {
	if long := cpCmd().Long; !strings.Contains(long, "bare TCP") {
		t.Errorf("cp help does not mention the bare TCP refusal:\n%s", long)
	}
}

// U3: a pull the daemon served and the client did not place still has a client
// line, with the digest the daemon's read line carries.
func TestCpPullThatIsNotPlacedPrintsItsLine(t *testing.T) {
	content := []byte("from the daemon\n")
	for name, tc := range map[string]struct {
		sum  string
		mode os.FileMode
	}{
		"digest mismatch": {cpSum([]byte("as read")), 0o700},
		"unwritable dir":  {cpSum(content), 0o500},
	} {
		newCPDaemon(t, cpServes(content, tc.sum))
		dir := t.TempDir()
		if err := os.Chmod(dir, tc.mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		out, err := runCP("lab:a.txt", filepath.Join(dir, "a.txt"))
		if err == nil {
			t.Fatalf("%s: the pull succeeded:\n%s", name, out)
		}
		if !strings.Contains(out, `"outcome":"failed"`) || !strings.Contains(out, tc.sum) {
			t.Errorf("%s: no client line for a served pull that was not placed:\n%s", name, out)
		}
	}
}

// O1, O3: the pull syncs the parent directory after it places the file. A
// directory that can be written and not read cannot be opened to be synced.
func TestCpPullSyncsTheParentDirectory(t *testing.T) {
	content := []byte("from the daemon\n")
	newCPDaemon(t, cpServes(content, cpSum(content)))
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	dst := filepath.Join(dir, "a.txt")
	out, err := runCP("lab:a.txt", dst)
	if err == nil || !strings.Contains(out, "could not be synced") {
		t.Errorf("a pull whose directory cannot be synced: err = %v, output %q; want it said", err, out)
	}
	if !strings.Contains(out, `"outcome":"unknown"`) {
		t.Errorf("the client's line does not say unknown:\n%s", out)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	wantFile(t, dst, string(content))
	wantOnly(t, dir, "a.txt")
}

// O1: Sync is called on the target's directory after the file is there, on the
// link path and on the rename path (--replace).
func TestCpPullCallsSyncOnTheDirectoryAfterPlacing(t *testing.T) {
	content := []byte("from the daemon\n")
	for name, flags := range map[string][]string{"link": nil, "rename": {"--replace"}} {
		newCPDaemon(t, cpServes(content, cpSum(content)))
		dir := t.TempDir()
		dst := filepath.Join(dir, "a.txt")
		if flags != nil {
			if err := os.WriteFile(dst, []byte("mine\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var synced []string
		real := fsyncFile
		fsyncFile = func(f *os.File) error {
			// What the name holds at the time of the sync.
			held, _ := os.ReadFile(dst)
			synced = append(synced, f.Name()+" holding "+string(held))
			return real(f)
		}
		out, err := runCP(append(append([]string{}, flags...), "lab:a.txt", dst)...)
		fsyncFile = real
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		if want := []string{dir + " holding " + string(content)}; !slices.Equal(synced, want) {
			t.Errorf("%s: Sync calls = %q, want %q", name, synced, want)
		}
	}
}

// The bytes sent are those of the file K1 judged. The file is reached through
// the directories the walk holds, so a path that changes once it has been walked
// changes nothing: the file that was walked is the one sent.
func TestCpPushOfASourceThatChangesWhileItIsReadSendsNoK1Bytes(t *testing.T) {
	ordinary, secret := []byte("ordinary text\n"), []byte("a private key\n")
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// Each row changes root/work/notes.txt once the path is resolved. The
	// secret is at root/credentials/notes.txt, a K1 path.
	swapParent := func(t *testing.T, root string) {
		must(t, os.Rename(filepath.Join(root, "work"), filepath.Join(root, "aside")))
		must(t, os.Symlink(filepath.Join(root, "credentials"), filepath.Join(root, "work")))
	}
	restoreParent := func(t *testing.T, root string) {
		must(t, os.Rename(filepath.Join(root, "work"), filepath.Join(root, "spent")))
		must(t, os.Rename(filepath.Join(root, "aside"), filepath.Join(root, "work")))
	}
	swapFile := func(t *testing.T, root string) {
		file := filepath.Join(root, "work", "notes.txt")
		must(t, os.Rename(file, file+".aside"))
		must(t, os.Symlink(filepath.Join(root, "credentials", "notes.txt"), file))
	}
	for name, row := range map[string]struct{ resolved, read func(*testing.T, string) }{
		"parent swapped":                  {resolved: swapParent},
		"parent swapped and swapped back": {resolved: swapParent, read: restoreParent},
		"file swapped for a link":         {resolved: swapFile},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for dir, content := range map[string][]byte{"work": ordinary, "credentials": secret} {
				must(t, os.Mkdir(filepath.Join(root, dir), 0o700))
				must(t, os.WriteFile(filepath.Join(root, dir, "notes.txt"), content, 0o600))
			}
			d := newCPDaemon(t, cpPutAnswers(cpSum(ordinary), len(ordinary)))
			was := cpPushStep
			t.Cleanup(func() { cpPushStep = was })
			cpPushStep = func(step string) {
				switch {
				case step == "resolved" && row.resolved != nil:
					row.resolved(t, root)
				case step == "read" && row.read != nil:
					row.read(t, root)
				}
			}
			out, err := runCP(filepath.Join(root, "work", "notes.txt"), "lab:copy.txt")
			if err != nil || !cpCarries(d, ordinary) {
				t.Errorf("the push of the file that was walked: err = %v, sent = %v\n%s", err, cpCarries(d, ordinary), out)
			}
			if cpCarries(d, secret) {
				t.Errorf("a request carried the bytes of the K1 file:\n%s", out)
			}
			if strings.Contains(out, cpSum(secret)) {
				t.Errorf("the client's output holds the digest of the K1 file:\n%s", out)
			}
		})
	}
}

// A source that is a link to nothing is an ordinary error, and nothing is sent.
func TestCpPushOfADanglingLinkSendsNothing(t *testing.T) {
	d := newCPDaemon(t, cpPutAnswers(cpSum(nil), 0))
	link := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.Symlink(filepath.Join(t.TempDir(), "nothing"), link); err != nil {
		t.Fatal(err)
	}
	out, err := runCP(link, "lab:copy.txt")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error %v, want one that says the file does not exist:\n%s", err, out)
	}
	if n := len(d.requests()); n != 0 {
		t.Errorf("%d requests reached the daemon, want none", n)
	}
}
