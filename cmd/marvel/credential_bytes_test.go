package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// put says how many bytes it sent: the value after surrounding whitespace is
// trimmed.
func TestCredentialPutPrintsTheBytesItSent(t *testing.T) {
	resolveFixture(t, false)
	received := make(chan []byte, 1)
	t.Setenv(config.SocketEnv, headerSocket(t, func(req daemonrpc.Request) daemonrpc.Response {
		var p daemonrpc.CredentialPutParams
		if err := json.Unmarshal(req.Params, &p); err == nil && req.Method == "credential.put" {
			received <- p.Value
		}
		return daemonrpc.Response{}
	}))
	file := filepath.Join(t.TempDir(), "v")
	if err := os.WriteFile(file, []byte("  mxfake-0042\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out := captureStdout(t, func() {
		cmd := credentialCmd()
		cmd.SetArgs([]string{"put", "bus", "--value-file", file})
		if err := cmd.Execute(); err != nil {
			t.Errorf("put: %v", err)
		}
	})

	if !strings.Contains(out, "11 bytes sent") {
		t.Errorf("put printed %q, want the count of 11 bytes sent", out)
	}
	if strings.Contains(out, "mxfake") || strings.Contains(out, "0042") {
		t.Errorf("put printed the value or a part of it: %q", out)
	}
	select {
	case got := <-received:
		if len(got) != 11 {
			t.Errorf("the daemon received %d bytes, want the 11 counted", len(got))
		}
	default:
		t.Error("the daemon received no credential.put")
	}
}

// The table's last column is the count held, "-" from a daemon that sends none.
func TestCredentialTableShowsTheByteCount(t *testing.T) {
	for _, tc := range []struct{ name, row, want string }{
		{"a count", `{"name":"bus","kind":"seat-secret","binding":"b","bytes":11}`, "11"},
		{"an older daemon", `{"name":"bus","kind":"seat-secret","binding":"b"}`, "-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := captureStdout(t, func() {
				if err := printCredentials(json.RawMessage("[" + tc.row + "]")); err != nil {
					t.Error(err)
				}
			})
			lines := strings.Split(strings.TrimSpace(out), "\n")
			if len(lines) < 2 {
				t.Fatalf("table = %q, want a header and a row", out)
			}
			head, row := strings.Fields(lines[0]), strings.Fields(lines[1])
			if head[len(head)-1] != "BYTES" {
				t.Errorf("last column = %q, want BYTES", head[len(head)-1])
			}
			if row[len(row)-1] != tc.want {
				t.Errorf("last cell = %q, want %q", row[len(row)-1], tc.want)
			}
		})
	}
}
