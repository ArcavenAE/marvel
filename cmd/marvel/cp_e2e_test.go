package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/daemon"
	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/shorttmp"
)

// The whole path: a real daemon on a scratch socket with an owner's policy, and
// the marvel cp command putting a file and getting it back. The policy checks
// ask a stand-in host, since a test cannot make a file another user owns.
func TestCpPutThenGetAgainstARealDaemon(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	home := shorttmp.Dir(t)
	t.Setenv("HOME", home)
	t.Setenv("MARVEL_HOME", filepath.Join(home, ".marvel"))
	// The daemon's tmux server, if it starts one, stays in this test's directory.
	t.Setenv("TMUX_TMPDIR", shorttmp.Dir(t))
	t.Setenv("TMUX", "")

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"policy", "jail", "cphome", "local"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	jail := filepath.Join(root, "jail")
	policy := filepath.Join(root, "policy", "cp.toml")
	doc := `enabled = true

[workspaces.ws]
jail = "` + jail + `"
directions = ["put", "get"]

[[workspaces.ws.callers]]
id = "local"
directions = ["put", "get"]
`
	if err := os.WriteFile(policy, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	audit := filepath.Join(root, "cphome", "log", "cp-audit.jsonl")
	d, err := daemon.NewWithOptions(daemon.Options{CP: daemon.CPWiring{
		PolicyPath:   policy,
		AuditFile:    audit,
		Home:         filepath.Join(root, "cphome"),
		RunDir:       filepath.Join(root, "cphome", "run"),
		CompanyStore: filepath.Join(root, "companies"),
		Host: &daemon.CPHost{
			UID: func() int { return os.Geteuid() + 1 },
			// Root owns every file but the reserved directory, which the daemon
			// makes itself (C13).
			OwnerOf: func(fi os.FileInfo) int {
				if fi.Name() == ".marvel-cp-tmp" {
					return os.Geteuid() + 1
				}
				return 0
			},
			Writable: func(string) (bool, error) { return false, nil },
		},
	}})
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	sock := filepath.Join(shorttmp.Dir(t), "d.sock")
	if err := d.Start(sock); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(d.Detach)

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

	const content = "put by one, got by another\n"
	src := filepath.Join(root, "local", "src.txt")
	dst := filepath.Join(root, "local", "dst.txt")
	if err := os.WriteFile(src, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runCP("--workspace", "ws", src, "lab:note.txt")
	if err != nil {
		t.Fatalf("marvel cp to the daemon: %v\n%s", err, out)
	}
	wantFile(t, filepath.Join(jail, "note.txt"), content)
	out, err = runCP("--workspace", "ws", "lab:note.txt", dst)
	if err != nil {
		t.Fatalf("marvel cp from the daemon: %v\n%s", err, out)
	}
	wantFile(t, dst, content)

	lines, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"outcome":"written"`, `"outcome":"read"`, `"caller":"local"`} {
		if !strings.Contains(string(lines), want) {
			t.Errorf("the audit file lacks %s:\n%s", want, lines)
		}
	}
}
